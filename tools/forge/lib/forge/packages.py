"""finish's opt-in package-command notice ([post_merge.packages]).

A repository whose [post_merge] command only syncs configuration (it installs no packages unattended) lists the paths
of its package lists: when the merged diff touches one, finish prints, after the post-merge loop, the explicit install
command for each machine the loop synced, to run there in its checkout. A machine the loop skipped gets none, with the
reason. No listed path changed, or no table, prints nothing."""
from __future__ import annotations

from dataclasses import dataclass
from pathlib import Path
from typing import Any

from .core import CONFIG, PackageNotice, Stop, run
from .jobs import compile_pattern, matcher, matches

KEYS = {"paths", "command"}
SHOWN = 5  # changed package paths named in the notice's first line


@dataclass(frozen=True)
class Synced:
    """One machine after the post-merge loop: the checkouts it synced, or why the loop skipped it."""
    name: str                    # "here" or the Machine line's name
    checkouts: tuple[str, ...]   # where the post-merge command ran (the first at the merge); empty when skipped
    skipped: str | None = None   # the loop's reason, when it skipped the machine


def parse_packages(post_merge: dict[str, Any]) -> PackageNotice | None:
    """The [post_merge.packages] table of a policy; None when absent."""
    if "packages" not in post_merge:
        return None
    table, where = post_merge["packages"], f"{CONFIG}: [post_merge.packages]"
    if not isinstance(table, dict) or set(table) != KEYS:
        keys = ", ".join(sorted(table)) if isinstance(table, dict) else type(table).__name__
        raise Stop(f"{where} needs exactly paths and command (got {keys})")
    paths, command = table["paths"], table["command"]
    if not (isinstance(paths, list) and paths and all(isinstance(p, str) and p for p in paths)
            and len(set(paths)) == len(paths)):
        raise Stop(f"{where}: paths must be a non-empty list of distinct patterns")
    if all(p.startswith("!") for p in paths):
        raise Stop(f"{where}: paths needs a pattern without ! (a negation only excludes)")
    for pattern in paths:
        try:
            compile_pattern(pattern.removeprefix("!"))
        except ValueError as error:
            raise Stop(f"{where}: unsupported path pattern {pattern!r}: {error}") from error
    if not (isinstance(command, str) and command.strip()):
        raise Stop(f"{where}: command must be the install command to print")
    return PackageNotice(tuple(paths), command)


def changed_packages(notice: PackageNotice, path: Path, merged: str) -> tuple[list[str], str | None]:
    """(listed paths the merge changed, None), from the default tip before the merge (the merge commit's first parent)
    to the merge commit, without rename detection; ([], why) when that diff cannot be read."""
    try:
        diff = run("git", "diff", "--name-only", "--no-renames", "-z", f"{merged}^1", merged, cwd=path, check=False)
    except (Stop, UnicodeError) as error:  # git missing or a path that is not UTF-8: a notice never fails a finish
        return [], " ".join(str(error).split())[:200] or type(error).__name__
    if diff.returncode != 0:
        return [], " ".join(diff.stderr.split())[:200] or f"git diff exit {diff.returncode}"
    compiled = matcher(notice.paths)
    return [p for p in diff.stdout.split("\0") if p and matches(compiled, p)], None


def package_notice(notice: PackageNotice | None, path: Path, merged: str, machines: list[Synced]) -> list[str]:
    """The `Packages` lines after the post-merge loop; none without the table or a listed path in the merge."""
    if notice is None:
        return []
    changed, unreadable = changed_packages(notice, path, merged)
    if unreadable:
        # Never silent: a diff that cannot be read may hide a package-list change.
        head = (f"Packages the merged diff {merged[:12]}^1..{merged[:12]} cannot be read ({unreadable}); a listed "
                f"package path may have changed")
    elif changed:
        shown = ", ".join(changed[:SHOWN]) + (f" and {len(changed) - SHOWN} more" if len(changed) > SHOWN else "")
        head = f"Packages the merge changes {shown} ([post_merge.packages] in {CONFIG})"
    else:
        return []
    lines = [f"{head}: the post-merge sync does not install packages; on each synced machine, in its checkout, run "
             f"`{notice.command}`"]
    for machine in machines:
        if machine.checkouts:
            lines.append(f"Packages {machine.name}: `{notice.command}` in {' or '.join(machine.checkouts)}")
        else:
            lines.append(f"Packages {machine.name}: none (skipped: {machine.skipped})")
    return lines
