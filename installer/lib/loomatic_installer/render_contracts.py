#!/usr/bin/env python3
"""Render the root contracts from contracts/ (shared fragments + one template per harness) and a user profile.

A template line `{{common/<name>.md}}` is replaced by that fragment. `{{<table>.<key>}}` takes a profile
value; a line starting `{{if bilingual}}` or `{{unless bilingual}}` is kept, without the prefix, only when
the user's and the lane language differ, or only when they are the same. The profile is
~/.config/loomatic/profile.toml (contracts/profile.example.toml documents it); a missing file, table or key takes
DEFAULTS. The committed contracts are the render without a profile (English, no owner model or
account); bootstrap renders the installed ones with the machine's profile. Edit contracts/, then run
`python3 installer/sync.py render-contracts --write`; without --write it only checks that the committed files are
current. `--print HARNESS [--profile PATH]` prints one render; `--installed [--home DIR]` checks the
installed contracts under a home against that home's profile.
"""
from __future__ import annotations

import argparse
import os
import re
import sys
import tomllib
from collections.abc import Callable
from pathlib import Path

ROOT = Path(__file__).resolve().parents[3]
SOURCE = ROOT / "contracts"
TARGETS = {
    "claude": ROOT / "dotfiles/claude/.claude/CLAUDE.md",
    "codex": ROOT / "dotfiles/codex/.codex/AGENTS.md",
    "pi": ROOT / "dotfiles/pi/.pi/agent/AGENTS.md",
    "antigravity": ROOT / "dotfiles/antigravity/.gemini/GEMINI.md",
}
# Where bootstrap installs each render, relative to the home it installs into.
INSTALLED = {
    "claude": ".claude/CLAUDE.md",
    "codex": ".codex/AGENTS.md",
    "pi": ".pi/agent/AGENTS.md",
    "antigravity": ".gemini/GEMINI.md",
}
PROFILE = ".config/loomatic/profile.toml"  # relative to the home
# Every profile value with its default; a profile may set only these.
DEFAULTS: dict[str, dict[str, str]] = {
    "language": {
        "user": "English",  # replies to the user
        "lane": "English",  # coordinator-lane traffic
    },
    "runtime": {  # the phrase naming account, model and effort in that harness's contract
        "claude": "model and effort from settings.json",
        "pi": "the model and thinking level in settings.json",
        "antigravity": "with the model in its settings.json",
    },
}
INCLUDE = re.compile(r"^\{\{(common/[a-z-]+\.md)\}\}$")
CONDITION = re.compile(r"^\{\{(if|unless) bilingual\}\}")
VALUE = re.compile(r"\{\{([a-z]+)\.([a-z]+)\}\}")
Profile = dict[str, dict[str, str]]


def parse_profile(text: str, origin: str = "profile") -> Profile:
    """The profile's values over DEFAULTS; an unknown table or key, or a value that is no non-empty string, fails."""
    try:
        data = tomllib.loads(text)
    except tomllib.TOMLDecodeError as error:
        raise ValueError(f"{origin}: invalid TOML ({error})") from None
    profile = {table: dict(values) for table, values in DEFAULTS.items()}
    for table, values in data.items():
        if table not in DEFAULTS or not isinstance(values, dict):
            raise ValueError(f"{origin}: unknown table [{table}] (known: {', '.join(DEFAULTS)})")
        for key, value in values.items():
            if key not in DEFAULTS[table]:
                raise ValueError(f"{origin}: unknown key {table}.{key} (known: {', '.join(DEFAULTS[table])})")
            if not isinstance(value, str) or not value.strip() or "{{" in value:
                raise ValueError(f"{origin}: {table}.{key} must be a non-empty string without '{{{{'")
            profile[table][key] = value
    return profile


def load_profile(path: Path | None) -> Profile:
    """The profile at `path`, or DEFAULTS when there is none; a link (even a broken one) or a non-file fails."""
    if path is None or not os.path.lexists(path):
        return parse_profile("")
    if path.is_symlink() or not path.is_file():
        raise ValueError(f"{path}: the profile must be a regular file")
    return parse_profile(path.read_text(), str(path))


def profile_path(home: Path) -> Path:
    """The home's profile (PROFILE; a link there is refused by load_profile)."""
    return home / PROFILE


def home_profile(home: Path) -> Profile:
    return load_profile(profile_path(home))


def installed_contract(repo: Path, home: Path, harness: str) -> bytes:
    """What bootstrap installs for `harness` into `home`: the render of repo's contracts/ with that home's profile."""
    return render(harness, repo / "contracts", home_profile(home)).encode()


def render_with(read: Callable[[str], str], harness: str, profile: Profile | None = None) -> str:
    """Render from `read` (a path under contracts/ -> its text): a checkout's files or a Git reference's blobs."""
    values = profile or parse_profile("")
    bilingual = values["language"]["user"] != values["language"]["lane"]
    expanded: list[str] = []
    for line in read(f"{harness}.md").splitlines():
        match = INCLUDE.match(line)
        expanded.extend(read(match.group(1)).rstrip("\n").split("\n") if match else [line])
    lines = []
    for line in expanded:
        if condition := CONDITION.match(line):
            if (condition.group(1) == "if") != bilingual:
                continue
            line = line[condition.end():]

        def value(match: re.Match[str]) -> str:
            table, key = match.groups()
            if key not in values.get(table, {}):
                raise ValueError(f"contracts/{harness}.md: unknown profile value {{{{{table}.{key}}}}}")
            return values[table][key]

        lines.append(VALUE.sub(value, line))
    return "\n".join(lines).rstrip("\n") + "\n"


def render(harness: str, source: Path = SOURCE, profile: Profile | None = None) -> str:
    return render_with(lambda name: (source / name).read_text(), harness, profile)


def installed_drift(home: Path) -> list[str]:
    """The installed contracts under `home` that differ from their render with that home's profile."""
    profile = home_profile(home)
    return [relative for harness, relative in INSTALLED.items()
            if (home / relative).is_file() and (home / relative).read_text() != render(harness, profile=profile)]


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--write", action="store_true", help="rewrite the committed contracts")
    mode.add_argument("--print", choices=sorted(TARGETS), metavar="HARNESS", dest="harness",
                      help="print one harness's render (" + ", ".join(TARGETS) + ")")
    mode.add_argument("--installed", action="store_true",
                      help="check the installed contracts under --home against that home's profile")
    parser.add_argument("--profile", type=Path, help="with --print: the profile to render with (default: none)")
    parser.add_argument("--home", type=Path, default=Path.home(), help="with --installed: the home (default: ~)")
    args = parser.parse_args()
    try:
        if args.harness:
            sys.stdout.write(render(args.harness, profile=load_profile(args.profile)))
            return 0
        if args.installed:
            drift = installed_drift(args.home)
            if drift:
                print("differ from the profile's render, run installer/sync.py install: " + ", ".join(drift), file=sys.stderr)
                return 1
            path = profile_path(args.home)
            print(f"installed contracts match {path if path.exists() else 'the defaults'}")
            return 0
    except ValueError as error:
        print(f"render_contracts: {error}", file=sys.stderr)
        return 2
    stale = []
    for harness, target in TARGETS.items():
        text = render(harness)
        if target.read_text() != text:
            if args.write:
                target.write_text(text)
                print(f"rendered {target.relative_to(ROOT)} ({len(text.encode())} bytes)")
            else:
                stale.append(str(target.relative_to(ROOT)))
    if stale:
        print("stale, edit contracts/ and run python3 installer/sync.py render-contracts --write: " + ", ".join(stale), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
